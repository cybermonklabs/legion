import { test } from "bun:test";
import { projectRecords, replacedChain, missingSince, type HostRecord, type HostRecordKind, type HostRecordPayloads, type NativeSessionPayload } from "./records";
import { savedFollows } from "./saved-follows";
import { decideDelivery } from "./identity";
import { ANSWER, BINDING, completion, found, HOUR, PERSON, T0 } from "./records-test-fixtures";
const opt = <K extends HostRecordKind>(id: string, kind: K, payload: HostRecordPayloads[K]) =>
  ({ format: 1, required: false, ...BINDING, id, recordedAt: T0, kind, payload }) as HostRecord<K>;
const news = (id: string, p: NativeSessionPayload) => opt(id, "native-session", p);
const view = (...r: HostRecord[]) => found(projectRecords(BINDING, r));
const own = (v: ReturnType<typeof view>) => { const o = replacedChain(v, "native")[0]; if (!o) throw new Error(); return (Number(missingSince(o)) - T0) / HOUR; };
const at = (id: string, t: number, outcome: never): HostRecord => { const r = completion({ sessionId: BINDING.sessionId, source: "dispatch", eventId: id }, outcome, id); return { ...r, payload: { ...r.payload, logStoredAt: t } } as HostRecord; };
test("pending end, then first list", () => {
  const v = view(news("w", { changes: [{ id: "W", topic: "t", kind: "unfollow" }] }), opt("l", "follow-change", { operation: "replace", topics: ["t"], native: { list: { topics: ["t"], at: { logId: "l", listSeq: "1" } } } } as never));
  console.log("A pending", [...v.native.changes.keys()], "follows", JSON.stringify(savedFollows(v).state));
});
test("refusal moves the time", () => {
  console.log("B connected 0h, handled 1h, refused 3h ->", own(view(news("c", { connectedAt: T0 }), at("h", T0 + HOUR, { kind: "passed-over", shown: false, reason: "x" } as never), at("r", T0 + 3 * HOUR, { kind: "refused", shown: false, reason: "no", refusal: { kind: "newer_format" } } as never))), "h");
});
test("retry of an unsent command", () => {
  const { edited_at: _, ...person } = PERSON.person;
  const r = completion({ ...PERSON, person: { ...PERSON.person, mode: "steer" } } as never, { kind: "answered-command", shown: false, answer: ANSWER } as never, "q");
  const v = view({ ...r, payload: { ...r.payload, owes: { id: "k", delivery: { resource: "comment", id: PERSON.person.id, attempt: 1, mode: "steer", replyFields: {}, issueKey: null, body: "!make" }, result: { body: "made", command_outcome: "ran" } } } } as never);
  const d = decideDelivery(v, { ...PERSON, person: { ...PERSON.person, mode: "steer", attempt: 2 } } as never, T0 + HOUR);
  console.log("C owed", [...v.native.owed.keys()], "| retry decided", d.kind, "| command", JSON.stringify([...v.commands.values()][0]).slice(0, 260));
});
