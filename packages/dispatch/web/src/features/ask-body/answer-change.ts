import type { Ask } from "@legion/contracts";
import { isViewer } from "../refs/actor";

export function mayChangeAnswer(
  ask: Pick<Ask, "answer" | "kind" | "state">,
  viewer: string | undefined
): boolean {
  return (
    ask.kind !== "approval" &&
    ask.state === "answered" &&
    ask.answer !== null &&
    isViewer({ id: ask.answer.user, kind: "user" }, viewer)
  );
}
