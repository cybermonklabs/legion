import {
  openCalls,
  type Session,
  type SessionAct,
  type SessionEvent,
  status,
} from "../../../src/native/session";
import { SESSION } from "../session-judge/context";
import { endsPresence } from "./ending";
import { gives, namesList, onTimeWith, savesNews, tells, turnsAway } from "./host-side";
import type { World } from "./world";
import { sendCall } from "./world-wire";

/** @internal Does what the library has decided, and gives the word that comes back. The host answers what comes in one step only after
 * all of it, and a call that the same step has given up again never goes out. */
export function carriesOut(
  world: World,
  act: SessionAct,
  step: readonly SessionAct[]
): (() => SessionEvent) | undefined {
  switch (act.kind) {
    case "call":
      if (openCalls(world.state).has(act.call)) sendCall(world, act.call, act.request);
      return undefined;
    case "give": {
      const word = gives(world, act.call, act.item);
      return word && (() => word);
    }
    case "save": {
      const { failed } = world.late;
      const asked = failed?.id === act.id ? failed.asked : world.host.changes;
      const save = { id: act.id, news: act.news, asked };
      if (!world.late.next.has("save")) return () => savesNews(world, save);
      world.late = { ...world.late, next: onTimeWith(world, "save"), save };
      return undefined;
    }
    case "whole":
      world.judge.asked();
      if (!world.late.next.has("whole")) return () => namesList(world);
      world.late = { ...world.late, next: onTimeWith(world, "whole"), isAsked: true };
      return undefined;
    case "tell":
      tells(
        world,
        act.notice,
        step.some(({ kind }) => kind === "save" || kind === "whole")
      );
      return undefined;
    case "sign-in-again":
      return () => ({ kind: "signed-in-again" });
    case "beat-by":
      world.beatBy = act.at;
      return undefined;
    case "line":
      if (act.what === "unsafe-receipt")
        world.judge.fail("4: the library's own check stops a receipt");
      if (act.what === "host_refused" && act.messageId !== undefined)
        turnsAway(world, act.messageId);
      return undefined;
    case "end-presence":
      endsPresence(world);
      return () => ({ kind: "presence-ended" });
    case "failed":
      throw act.error;
    default:
      return undefined;
  }
}

const reachesOf = (state: Session): number => status(state).reads["reach"] ?? 0;

/** @internal The library counts why each read goes. One that names no number goes for the connection, for a copy that was dropped or for
 * a mailbox that is in doubt, and never for a higher number. */
export function countsReads(world: World, before: Session, acts: readonly SessionAct[]): void {
  const numbered = acts.filter(
    (act) =>
      act.kind === "call" && act.request.verb === "mail" && act.request.request.after.has(SESSION)
  );
  if (reachesOf(world.state) - reachesOf(before) > numbered.length)
    world.judge.fail("status: a read without a number counts as one for a higher number");
}
