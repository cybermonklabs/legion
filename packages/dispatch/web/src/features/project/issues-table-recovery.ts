import { useCallback, useEffect, useRef, useState } from "react";
import { actionWriteBegins, type WritePress } from "../../components/focus-place";
import { newSendKey } from "../../lib/send-key";
import { useWrites } from "../writes/write-store";
import { readTableAction, type TableAction, writeTableAction } from "./issues-table-action-storage";

export function stepsByWriteKey(writes: TableAction["writes"]): ReadonlyMap<string, string> {
  return new Map(Object.entries(writes).map(([step, key]) => [key, step]));
}

export function useTableRecovery(project: string, report: (text: string) => void) {
  const writes = useWrites();
  const [action, setAction] = useState(() => readTableAction(project));
  const current = useRef(action);
  const alive = useRef(true);
  const reportRef = useRef(report);
  reportRef.current = report;
  const owned = useRef(new Map<number, { issue: string; step?: string; action?: string }>());
  const failed = useRef(new Map<number, string>());
  const remember = useCallback(
    (next: TableAction | undefined) => {
      writeTableAction(project, next);
      current.current = next;
      if (alive.current) setAction(next);
    },
    [project]
  );
  useEffect(() => {
    alive.current = true;
    current.current = readTableAction(project);
    setAction(current.current);
    const observeRows = () => {
      let record = current.current;
      if (!record) return;
      const steps = stepsByWriteKey(record.writes);
      for (const row of writes.rows()) {
        const step: string | undefined =
          steps.get(row.key) ??
          (owned.current.get(row.id)?.action === record.id
            ? owned.current.get(row.id)?.step
            : undefined);
        if (!step) continue;
        owned.current.set(row.id, { issue: row.label, step, action: record.id });
        if (record.writes[step] !== row.key) {
          record = { ...record, writes: { ...record.writes, [step]: row.key } };
          remember(record);
        }
      }
    };
    const observe = writes.subscribe(observeRows);
    observeRows();
    const outcome = writes.onOutcome((event) => {
      if (!owned.current.has(event.write.id)) return;
      const record = readTableAction(project);
      if (record?.id === current.current?.id) {
        current.current = record;
        setAction(record);
      }
      if (event.kind === "refused") {
        failed.current.set(
          event.write.id,
          owned.current.get(event.write.id)?.issue ?? event.write.label
        );
      } else if (failed.current.delete(event.write.id)) {
        const ofAction =
          current.current !== undefined &&
          owned.current.get(event.write.id)?.action === current.current.id;
        reportRef.current(
          failed.current.size
            ? `Changes not saved: ${[...failed.current.values()].join(", ")}. Retry them in Pending changes.`
            : event.kind === "discarded"
              ? "The failed change was discarded."
              : ofAction
                ? "The retried changes are saved. Finish the interrupted action to complete its remaining steps."
                : "All changes saved."
        );
      }
      if (event.kind === "discarded") {
        const owner = owned.current.get(event.write.id);
        const held = current.current;
        if (
          owner?.step &&
          held &&
          owner.action === held.id &&
          held.writes[owner.step] !== undefined
        ) {
          const { [owner.step]: _discarded, ...rest } = held.writes;
          remember({ ...held, writes: rest });
        }
      }
      if (event.kind !== "refused") owned.current.delete(event.write.id);
    });
    return () => {
      alive.current = false;
      observe();
      outcome();
    };
  }, [project, writes, remember]);

  const active = (id: string) => alive.current && current.current?.id === id;
  return {
    action,
    current,
    active,
    begin: (keys: readonly string[]) => {
      const next: TableAction = {
        id: newSendKey(),
        kind: "startNext",
        project,
        keys,
        startedAt: Date.now(),
        writes: {},
      };
      remember(next);
      return next;
    },
    record: (steps: Readonly<Record<string, string>>, id: string) => {
      const held = current.current;
      if (held?.id === id && Object.keys(steps).length)
        remember({ ...held, writes: { ...held.writes, ...steps } });
    },
    watch: (key: string, issue: string) => {
      const row = writes.rows().find((value) => value.key === key);
      if (row) owned.current.set(row.id, { ...owned.current.get(row.id), issue });
    },
    settle: async (record: TableAction, press: WritePress) => {
      const steps = stepsByWriteKey(record.writes);
      for (const { id } of writes.rows().filter((row) => steps.has(row.key))) {
        const row = writes.rows().find((current) => current.id === id);
        if (row === undefined) continue;
        const { promise: landed, resolve, reject } = Promise.withResolvers<void>();
        const unsubscribe = writes.onOutcome((event) => {
          if (event.write.id !== id) return;
          unsubscribe();
          if (event.kind === "landed") resolve();
          else
            reject(
              event.kind === "refused" ? event.refusal : new Error(`${row.label} was discarded.`)
            );
        });
        if (row.status === "refused") {
          actionWriteBegins(press);
          writes.retry(id);
        }
        await landed;
      }
    },
    dismiss: () => remember(undefined),
  };
}
