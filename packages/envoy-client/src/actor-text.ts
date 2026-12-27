import {
  type Actor,
  actorActText,
  serviceSubjectLabel,
  type WrittenActor,
} from "@legion/contracts";

export function actorText(actor: Actor | WrittenActor): string {
  if (actor.kind === "user") {
    return actorActText(`user ${actor.id}`, actor.act);
  }
  const service = actor.kind === "session" ? actor.service : undefined;
  if (service === undefined) {
    return `${actor.kind} ${actor.id}`;
  }
  return `${actor.kind} ${actor.id} (as ${serviceSubjectLabel(service)})`;
}

export function deletedMark(at: string, by: Actor | WrittenActor | null | undefined): string {
  return `Deleted by ${by == null ? "its author" : actorText(by)} at ${at}`;
}

export function editedMark(at: string): string {
  return `edited ${at}`;
}

export function withEditedMark(words: string, at: string | null | undefined): string {
  return at == null ? words : `${words} · ${editedMark(at)}`;
}
