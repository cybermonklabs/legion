import type {
  HeartbeatMailRequest,
  SessionListResult,
  SessionMailPage,
} from "@legion/contracts/envoy-native";
import { heartbeatFence, heartbeatMail, type SessionRequest } from "../../../src/native/session";
import { SESSION, sees } from "../session-judge/context";
import { UNNAMED } from "../session-judge/dropped";
import { withOne } from "../session-judge/host";
import type { Copy } from "../session-judge/judge";
import { isOfNoUse } from "../session-judge/page-place";
import type { SessionAnswer } from "../session-judge/types";
import type { Delivery } from "../session-mail/types";
import { observesLists } from "./list-stores";
import { kindOf } from "./open";
import { awaited, type Link, type Way, withoutRepeats } from "./ways";
import {
  answerOf,
  heartbeatAnswerOf,
  heartbeatOf,
  idOf,
  liveOf,
  mustAnswer,
  requestOf,
} from "./wire";
import type { World } from "./world";

const LONGEST_PAUSE_MS = 37_500;

export function sendCall(world: World, call: number, request: SessionRequest): void {
  const { link } = world;
  if (link === undefined) {
    world.judge.fail("limits: a call goes out while no connection stands");
    return;
  }
  const frame = requestOf(world.program, link.level, call, request);
  const opens = kindOf(request, world.judge.isListed);
  world.outward?.push(request);
  world.calls += 1;
  world.judge.wire(request.verb, frame, world);
  if (request.verb === "mail") world.reads += 1;
  world.judge.sent(call, request, String.fromCharCode(...frame.body.subarray(50)), world);
  world.unanswered = new Map(world.unanswered).set(awaited(request), { call });
  if (request.verb === "refuse") {
    const name = `${request.request.mailbox_id}/${request.request.seq}`;
    const before = world.refusalLinks.get(name);
    if (before !== undefined && before !== link.name) world.reach("a refusal that crosses a break");
    world.refusalLinks = new Map(world.refusalLinks).set(name, link.name);
  }
  const { service } = world;
  service.send(link.name, frame);
  const asked = service.asked.length - 1;
  world.ways = [
    ...world.ways,
    { kind: "request", link, verb: request.verb, call, asked, request, opens },
  ];
}

export function closeLink(world: World, link: Link): void {
  const { service } = world;
  service.disconnect(link.name);
  for (let i = world.ways.length - 1; i >= 0; i -= 1) {
    const way = world.ways[i];
    if (way?.link.name !== link.name) continue;
    service.settings.isAway = true;
    runFrame(world, i);
    service.settings.isAway = false;
  }
}

function runFrame(world: World, i: number): Way {
  const way = world.ways[i];
  if (way === undefined) throw new Error("no such frame is on its way");
  world.ways = world.ways.filter((other) => other !== way);
  world.own.runs(i, way.kind === "answer" ? way.asked : undefined);
  return way;
}

export function arrive(world: World, i: number): void {
  const { service } = world;
  const way = runFrame(world, i);
  observesLists(world);
  if (way.kind !== "request") throw new Error("no request is there");
  const pending = world.own.plain.pending.slice(world.ways.length);
  if (pending.filter((item) => item.kind === "delivery" && item.call === way.asked).length !== 1)
    throw new Error("the service gave no answer");
  for (const item of pending) {
    if (item.kind !== "delivery") throw new Error("a request came between");
    if (item.call === way.asked) world.ways = [...world.ways, { ...way, kind: "answer" }];
    else {
      const link = [world.link, world.old].find((link) => link?.name === item.frame.connection);
      if (link === undefined) throw new Error("a live copy for a closed connection");
      world.ways = [...world.ways, { kind: "live", link }];
    }
  }
  if (
    way.verb === "receipt" &&
    way.request.verb === "receipt" &&
    way.request.request.mailbox_id === world.store
  )
    world.judge.placed(service.place(SESSION).seq, way.link.level, world);
}

export function receive(world: World, i: number, isDamaged = false): void {
  const { service } = world;
  const way = runFrame(world, i);
  const [frame] = service.drain();
  if (frame === undefined) throw new Error("nothing came");
  hear(world, way, frame, isDamaged);
  world.settle();
}

function hear(world: World, way: Way, frame: Delivery, isDamaged = false): void {
  const isPresent = way.link.name === world.link?.name;
  if (way.kind === "live") {
    const { own, live } = liveOf(way.link.level, frame);
    if (isPresent) {
      const isLeft = world.leftStores.has(live.mailbox_id);
      const isFirst = world.heardStore !== live.mailbox_id;
      const id = "message_id" in live.copy ? live.copy.message_id : undefined;
      if (!isLeft) hearStore(world, live.mailbox_id);
      world.judge.live(live.mailbox_id, live.copy.seq, isDamaged ? UNNAMED : id);
      if (!isDamaged) world.judge.liveCopy(live, own, world, isFirst);
    }
    const mailbox = { id: live.mailbox_id, seq: live.copy.seq };
    const connection = way.link.version;
    world.take(
      isDamaged
        ? { kind: "live-unreadable", own, mailbox, connection }
        : { kind: "live", own, live, connection }
    );
    return;
  }
  if (way.verb === "heartbeat") {
    const mail = heartbeatAnswerOf(way.call, frame.body);
    if (isPresent) {
      observesLists(world);
      world.judge.beaten(mail, way.call, world.now);
      if (mail?.state === "known") hearStore(world, mail.mailbox_id);
    }
    world.take({
      kind: "heartbeat",
      fence: way.fence,
      regular: true,
      ...(mail === undefined ? {} : { mail }),
    });
    return;
  }
  const answer = answerOf(way.verb, frame.body);
  if (answer === undefined) throw new Error("the service's answer cannot be read");
  mustAnswer(way.call, answer);
  hearAnswer(world, way, answer);
}

type Answer =
  | Extract<SessionAnswer, { readonly refusal: unknown }>["refusal"]
  | SessionListResult
  | "no list";

/** @internal The library hears this answer to a call that reaches no store. */
export function answersWith(world: World, i: number, answer: Answer): void {
  world.service.settings.isAway = true;
  const way = runFrame(world, i);
  world.service.settings.isAway = false;
  if (way.kind !== "request" || way.verb === "heartbeat") throw new Error("no such call is out");
  const request_id = idOf(way.call);
  const noList = { status: "no_list", last_write: null } as const;
  const heard = answer === "no list" ? noList : answer;
  hearAnswer(
    world,
    way,
    "status" in heard ? { request_id, result: heard } : { request_id, refusal: heard }
  );
  world.settle();
}

/** @internal The library hears the page at `i` with this change. */
export function receivesChanged(
  world: World,
  i: number,
  change: (page: SessionMailPage) => SessionMailPage
): void {
  const way = runFrame(world, i);
  const [frame] = world.service.drain();
  if (frame === undefined || way.kind !== "answer" || way.verb === "heartbeat")
    throw new Error("nothing came");
  const answer = answerOf(way.verb, frame.body);
  if (answer === undefined) throw new Error("the service's answer cannot be read");
  const { request_id } = answer;
  const page = "result" in answer && "copies" in answer.result ? answer.result : undefined;
  hearAnswer(world, way, page === undefined ? answer : { request_id, result: change(page) });
  world.settle();
}

/** @internal The last refusal that has had its answer gets another one, under the same request. */
export function answersAgain(world: World): boolean {
  const way = world.heardRefusal;
  if (way === undefined || way.kind === "live") return false;
  world.heardRefusal = undefined;
  const answer = { request_id: idOf(way.call), result: { status: "refused" } } as const;
  world.take({ kind: "answer", call: way.call, answer });
  world.settle();
  return true;
}

function hearAnswer(
  world: World,
  way: Exclude<Way, { readonly kind: "live" } | { readonly verb: "heartbeat" }>,
  answer: SessionAnswer
): void {
  if (isOfNoUse(answer, way.request))
    world.judge.answered(way.call, answer, way.request, [], world);
  else if (way.link.name === world.link?.name) {
    hasAnswer(world, awaited(way.request), way.call);
    const store =
      "refusal" in answer
        ? answer.refusal.mailbox_id
        : "mailbox_id" in answer.result
          ? answer.result.mailbox_id
          : undefined;
    if (store !== undefined && !(way.verb === "mail" && world.judge.isAmbiguous(way.call, store)))
      hearStore(world, store);
    const reads = world.ways.flatMap((other) =>
      other.kind !== "live" && other.verb === "mail" ? [other.call] : []
    );
    world.judge.answered(way.call, answer, way.request, reads, world);
    if (store !== undefined && world.leftStores.has(store) && world.judge.standsAt(store)) {
      world.leftStores = new Set([...world.leftStores].filter((other) => other !== store));
      hearStore(world, store);
    }
    if (way.verb === "mail" && "result" in answer && "copies" in answer.result)
      hearPage(world, way.request, answer.result);
    if (way.request.verb === "refuse") {
      world.heardRefusal = way;
      const { mailbox_id, seq } = way.request.request;
      if ("result" in answer) world.unanswered = withoutRepeats(world, way.request.request);
      world.refusalLinks = new Map(
        [...world.refusalLinks].filter(([name]) => name !== `${mailbox_id}/${seq}`)
      );
    }
  }
  world.take({ kind: "answer", call: way.call, answer });
}

function hasAnswer(world: World, name: string, call: number): void {
  const newest = world.unanswered.get(name);
  if (newest === undefined) return;
  const unanswered = new Map(world.unanswered);
  if (newest.call === call) unanswered.delete(name);
  else unanswered.set(name, { call: newest.call, until: world.now + LONGEST_PAUSE_MS });
  world.unanswered = unanswered;
}

function hearStore(world: World, store: string): void {
  if (world.leftStores.has(store)) return;
  const isNews = world.heardStore !== "" && world.heardStore !== store;
  if (isNews) world.leftStores = withOne(world.leftStores, world.heardStore);
  world.heardStore = store;
  if (isNews) world.unanswered = new Map([...world.unanswered].filter(([verb]) => verb === "list"));
  if (isNews && world.host.open.length > 0) world.reach("a restore with open calls");
}

function hearPage(world: World, request: SessionRequest, page: SessionMailPage): void {
  if (page.copies.length > 0 || request.verb !== "mail") return;
  const from = request.request.after.get(SESSION) ?? world.service.place(SESSION).seq;
  const through = page.through.get(SESSION)?.seq ?? 0n;
  const isHidden = ({ store, seq, project }: Copy) =>
    store === page.mailbox_id && seq > from && seq <= through && !sees(world.level, project);
  if (world.copies.some(isHidden)) world.reach("a page of hidden copies only");
}

function atHost(world: World): HeartbeatMailRequest {
  const { mailbox_id, at_host } = heartbeatMail(world.state);
  if (mailbox_id !== undefined && at_host !== undefined) return { mailbox_id, at_host };
  if (mailbox_id !== undefined || at_host !== undefined)
    throw new Error("a heartbeat names a mailbox without its copies, or copies without a mailbox");
  return {};
}

export function sendBeat(world: World): void {
  const { link } = world;
  if (link === undefined) throw new Error("no connection stands");
  world.beats += 1;
  world.beatBy = undefined;
  const { service } = world;
  world.judge.beats(world.beats, world.now);
  service.send(link.name, heartbeatOf(world.program, link.level, world.beats, atHost(world)));
  world.ways = [
    ...world.ways,
    {
      kind: "request",
      link,
      verb: "heartbeat",
      call: world.beats,
      asked: service.asked.length - 1,
      fence: heartbeatFence(world.state, world.now),
    },
  ];
}
