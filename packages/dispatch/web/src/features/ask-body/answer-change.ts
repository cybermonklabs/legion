import type { Ask } from "../../api/types";
import { isViewer } from "../refs/actor";

/** Whether the viewer may change an ask's answer, as the Inbox's Change answer allows: an
    answered question, not an approval, whose answer the viewer gave. */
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
