import type { DispatchEvent } from "../../api/types";
import { roleName } from "../activity-strip/design-words";

export interface EventWho {
  readonly kind: "agent" | "dispatch" | "legion" | "other" | "person";
  readonly label: string;
  readonly session: string | null;
  readonly title: string | undefined;
}

export function eventWho(
  actor: DispatchEvent["actor"],
  names: ReadonlyMap<string, string>
): EventWho {
  if (actor.kind === "user") {
    return {
      kind: "person",
      label: actor.id.split("@")[0] ?? actor.id,
      session: null,
      title: actor.id,
    };
  }
  if (actor.kind !== "session") {
    return { kind: "dispatch", label: "Dispatch", session: null, title: undefined };
  }
  const title = actor.origin?.session_title ?? actor.id;
  const named = names.get(actor.id);
  if (named !== undefined) return { kind: "agent", label: named, session: actor.id, title };
  const role = actor.act?.agent;
  if (role !== undefined && role !== "") {
    return { kind: "agent", label: roleName(role), session: actor.id, title };
  }
  if (actor.service !== undefined && actor.service !== "") {
    return { kind: "legion", label: "Legion", session: null, title };
  }
  return { kind: "other", label: "other agent", session: actor.id, title };
}
