import { test } from "bun:test";
import { projectRecords, replacedChain, missingSince, type HostRecord, type HostRecordKind, type HostRecordPayloads, type NativeSessionPayload } from "./records";
import { ANSWER, BINDING, completion, found, HOUR, PERSON, T0 } from "./records-test-fixtures";
const opt = <K extends HostRecordKind>(id: string, kind: K, payload: HostRecordPayloads[K]) =>
  ({ format: 1, required: false, ...BINDING, id, recordedAt: T0, kind, payload }) as HostRecord<K>;
const news = (id: string, p: NativeSessionPayload) => opt(id, "native-session", p);
const view = (...r: HostRecord[]) => found(projectRecords(BINDING, r));
const handled = (id: string, logStoredAt: number): HostRecord => {
  const r = completion({ sessionId: BINDING.sessionId, source: "dispatch", eventId: id }, { kind: "passed-over", shown: false, reason: "late" }, id);
  return { ...r, payload: { ...r.payload, logStoredAt } } as HostRecord;
};
test("A replaced, taken, ran again, replaced again", () => {
  const v = view(
    news("1", { replaces: [{ session: "A", path: "native", connectedAt: T0, lastHandledStoredAt: T0 }] }),
    news("2", { replaced: [{ session: "A", answer: "taken" }] }),
    news("3", { replaces: [{ session: "A", path: "native", connectedAt: T0, lastHandledStoredAt: T0 + 9 * HOUR }] }));
  console.log("1 second replacement:", JSON.stringify(v.native.replaced), "pending in chain:", replacedChain(v, "native").length - 1);
});
test("inherited mail moves the time", () => {
  const v = view(news("c", { connectedAt: T0 }), handled("own-0900", T0 + HOUR), handled("of-A-1100", T0 + 3 * HOUR));
  const own = replacedChain(v, "native")[0]; if (!own) throw new Error();
  console.log("2 missing since (own mail unread from +2h):", (Number(missingSince(own)) - T0) / HOUR, "h");
});
test("answer before its change", () => {
  const v = view(news("a", { answered: ["x"] }), news("b", { changes: [{ id: "x", topic: "t", kind: "follow" }] }));
  console.log("3 change after its answer still pending:", v.native.changes.size);
});
test("owes", () => {
  const r = completion(PERSON, { kind: "answered-side-question", shown: true, answer: ANSWER }, "q");
  const o = { id: "k", delivery: {} as never, result: { body: "hi" } };
  try { const v = view({ ...r, payload: { ...r.payload, owes: { ...o, delivery: { kind: "x" } as never } } } as HostRecord); console.log("4 owed", [...v.native.owed.keys()], "outcome", JSON.stringify(v.completions[0]?.outcome)); } catch (e) { console.log("4", String(e).slice(0, 300)); }
});
test("1001 names", () => {
  const v = view(...Array.from({ length: 1500 }, (_, i) => news(`n${i}`, { replaces: [{ session: `s${i}`, path: "native" as const }] })));
  console.log("5 names kept", v.native.replaced.length, "newest", v.native.replaced[0]?.session);
});
