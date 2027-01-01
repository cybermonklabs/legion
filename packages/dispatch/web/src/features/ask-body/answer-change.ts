import type { Ask } from "../../api/types";
import { isViewer } from "../refs/actor";

export function mayChangeAnswer(
  ask: Pick<Ask, "answer" | "kind" | "state">,
  viewer: string | undefined
): boolean {
  return (
    ask.state === "answered" &&
    ask.answer !== null &&
    (ask.kind !== "approval" || ask.answer.act != null) &&
    isViewer({ id: ask.answer.user, kind: "user" }, viewer)
  );
}
