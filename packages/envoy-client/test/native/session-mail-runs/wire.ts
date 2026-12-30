import type { RunCall } from "./client";
import { ms } from "./clock";
import { readAnswer, readCall, readLive } from "./events";
import type { Sent } from "./fanout";
import { wayOf } from "./faults";
import { SESSION } from "./messages";
import type { Player } from "./player";
import type { Running } from "./program";
import { serve } from "./service";

/** Takes one request of the library to the service and back, by what the fault at this place makes of it. */
export function sendCall(
  player: Player,
  program: Running,
  call: RunCall,
  answer: (body: string) => void
): void {
  if (program.isGone) return;
  const now = player.clock.now();
  const { verb, connection, context, body } = call;
  const read = readCall(verb, body);
  const event = { ...read, id: player.nextId(), at: now, connection, context };
  player.tell({ kind: "call", call: event });
  const fault = player.reach(verb);
  const { service, times } = player;
  const { hindrances } = service;
  const way = wayOf(
    fault,
    player.runs.world,
    times,
    call,
    () => service.stores,
    answerAfter(player)
  );
  const wasOn = program.connection;
  const isLost = () => wasOn === undefined || wasOn.number !== connection || wasOn.isBroken;
  if (isLost()) return;
  const reply = (text: string): void => {
    if (program.isGone || isLost()) return;
    player.tell({ kind: "answer", call: event, answered: readAnswer(verb, text) });
    answer(text);
    player.settle();
  };
  for (const { at, answerAt } of way.served) {
    player.after(at, () => {
      if (player.clock.now() < hindrances.awayUntil) return;
      player.tell({ kind: "serve", call: event });
      const text = serve(service, call, player.clock.now());
      if (answerAt === undefined) return;
      player.after(answerAt - at, () => reply(way.change?.(text) ?? text));
    });
  }
  for (const { at, text } of way.others) player.after(at, () => reply(text));
  if (way.breaksAt !== undefined) player.after(way.breaksAt, () => player.breakConnection());
  if (way.crashesAt !== undefined) {
    player.after(way.crashesAt, () => !program.isGone && player.crash());
  }
}

function answerAfter(player: Player): number {
  const { slow } = player.service.hindrances;
  const isSlow = slow !== undefined && player.clock.now() < slow.until;
  return isSlow ? slow.answerAfter : ms(player.runs.world.answer_after);
}

/** Sends a live copy to the program, if it listens under the context for which fan-out has made it. */
export function sendLive(player: Player, { context, text }: Sent): void {
  const program = player.program;
  const connection = program?.connection;
  if (program === undefined || connection === undefined || !connection.isListening) return;
  const { hindrances } = player.service;
  if (!hindrances.isLiveUp || connection.rights.context !== context) return;
  const { world } = player.runs;
  const fault = player.reach("live");
  const deliver = (): void => {
    if (program.isGone) return;
    const copy = { connection: connection.number, ...text };
    const subject = text.headers.find(([name]) => name === "Nats-Subject")?.[1] ?? "";
    const isOwn = subject.includes(SESSION);
    player.tell({ kind: "live", copy, read: readLive(copy), isOwn });
    program.client.live(copy);
    player.settle();
  };
  if (fault === "live_lost") return;
  const wait = ms(world.live_after) + (fault === "live_late" ? ms(world.live_late) : 0);
  player.after(wait, deliver);
  if (fault === "live_twice") player.after(wait + ms(world.twice_after), deliver);
}
