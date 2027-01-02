import type { Actor, ActorAct, WrittenActorAct } from "./dispatch-api";
import { serviceSubjectLabel } from "./dispatch-api-constants";

const COMMAND_BAR_AGENT = "command-bar";
const DISPATCH_AGENT = "dispatch";

export function actorActText(person: string, act: ActorAct | WrittenActorAct | undefined): string {
  if (act === undefined) {
    return person;
  }
  if (act.agent === COMMAND_BAR_AGENT) {
    return act.token_name !== undefined && act.token_name !== ""
      ? `${person}, through the command bar with token ${act.token_name}`
      : `${person}, through the command bar`;
  }
  if (act.session !== undefined && act.session !== "") {
    return `${person}, acting through session ${act.session}`;
  }
  if (act.token_name !== undefined && act.token_name !== "") {
    return `${person}, acting through token ${act.token_name}`;
  }
  return person;
}

export function carriedByDispatch(act: ActorAct | WrittenActorAct | undefined): boolean {
  return act?.agent === DISPATCH_AGENT;
}

export function answererText(person: string, act: ActorAct | WrittenActorAct | undefined): string {
  return carriedByDispatch(act) ? `${person}, carried over by Dispatch` : actorActText(person, act);
}

export function isLegionDaemonSession(id: string): boolean {
  return id.startsWith("legion-daemon:");
}

export function shortSessionId(id: string): string {
  return isLegionDaemonSession(id) ? id : `session:${id.slice(0, 8)}…`;
}

export function sessionLabel(sessionId: string, title: string | undefined): string {
  const trimmed = title?.trim() ?? "";
  return trimmed === "" ? shortSessionId(sessionId) : trimmed;
}

export function actorName(actor: Actor, titles?: ReadonlyMap<string, string>): string {
  if (actor.kind !== "session") {
    return actor.id;
  }
  const live = titles?.get(actor.id)?.trim();
  return sessionLabel(
    actor.id,
    live === undefined || live === "" ? actor.origin?.session_title : live
  );
}

export function actorAttribution(actor: Actor): string {
  if (actor.kind !== "session") {
    return "";
  }
  if (actor.owner !== undefined) {
    return ` (for ${actor.owner})`;
  }
  return actor.service === undefined ? "" : ` (as ${serviceSubjectLabel(actor.service)})`;
}

export function actorLabel(actor: Actor, titles?: ReadonlyMap<string, string>): string {
  return `${actorName(actor, titles)}${actorAttribution(actor)}`;
}
