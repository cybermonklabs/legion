import { test } from "bun:test";
import { projectRecords, type HostRecord, type HostRecordKind, type HostRecordPayloads, type NativeSessionPayload } from "./records";
import { savedFollows } from "./saved-follows";
import { decideDelivery } from "./identity";
import { ANSWER, BINDING, completion, found, HOUR, PERSON, T0 } from "./records-test-fixtures";
const opt = <K extends HostRecordKind>(id: string, kind: K, payload: HostRecordPayloads[K]) =>
  ({ format: 1, required: false, ...BINDING, id, recordedAt: T0, kind, payload }) as HostRecord<K>;
const view = (...r: HostRecord[]) => found(projectRecords(BINDING, r));
const step = { answered: [], list: { topics: ["t"], at: { logId: "l", listSeq: "1" } } } as NativeSessionPayload;
test("same bytes again after a removal", () => {
  const first = { ...opt("list-1", "follow-change", { operation: "replace", topics: ["t"], native: step } as never) } as HostRecord;
  const removed = opt("gone", "follow-change", { operation: "change", added: {}, removed: { topics: ["t"] } } as never) as HostRecord;
  for (const [name, list] of [["once", [first, removed]], ["again", [first, removed, first]]] as const) {
    try { const v = view(...list); console.log(name, "follows", JSON.stringify(savedFollows(v).state), "native list", JSON.stringify(v.native.list?.topics)); }
    catch (e) { console.log(name, String(e).slice(0, 400)); }
  }
});
