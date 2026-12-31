import type { SessionMessageCopy } from "@legion/contracts/envoy-native";
import { readSessionCopy } from "../../../src/native/read-session-copy";
import { pause } from "../../../src/native/wait";
import { taskSubagentAddress } from "../../../src/task-subagent-address";
import { envelopeText } from "../envelope-text";
import { SESSION } from "../session-judge/context";

export const BOUNDARIES = [
  "own direct-address capabilities",
  "a named wait's one-day bound",
] as const;

export function boundaryFaults(name: string): readonly string[] | undefined {
  if (name === BOUNDARIES[1]) {
    const day = 86_400_000;
    return [0, 0.5, 0.999999].some((value) => pause(30 * day, 0, () => value).until > day)
      ? ["boundary: a service-named wait exceeds one day after jitter"]
      : [];
  }
  if (name !== BOUNDARIES[0]) return undefined;
  const faults: string[] = [];
  const child = taskSubagentAddress(SESSION, "child");
  if (child === undefined) throw new Error("invalid boundary fixture");
  for (const address of [SESSION, child]) {
    for (const project of ["ACME", ""]) {
      for (const delivery of [undefined, { mode: "steer" }, { mode: "btw" }, 3]) {
        const body = JSON.parse(envelopeText("direct mail"));
        if (delivery !== undefined) body.payload = JSON.stringify({ delivery });
        const copy: SessionMessageCopy = {
          session: SESSION,
          seq: 1n,
          before: 0n,
          log_id: "log-1",
          log_seq: 2n,
          list_seq: 1n,
          message_id: "a".repeat(64),
          kind: "message",
          first_at: 0,
          publication_digest: "b".repeat(64),
          publisher: "publisher",
          mention_dedupe_keys: new Map(),
          origin_subject: `notifications.agent.${project || "_"}.${address}`,
          origin_project: project,
          body: JSON.stringify(body),
        };
        const reading = readSessionCopy(SESSION, copy, ["steer"]);
        const shouldPass =
          delivery === undefined || (typeof delivery === "object" && delivery.mode === "steer");
        if (
          shouldPass
            ? reading.kind !== "message"
            : reading.kind !== "refused" || reading.reason.kind !== "host_refused"
        )
          faults.push("boundary: own direct mail bypasses the host's delivery capabilities");
      }
    }
  }
  return [...new Set(faults)];
}
