import { useQuery } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState } from "react";
import { ApiError } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { actionWriteBegins, type WritePress } from "../../components/focus-place";
import { newSendKey } from "../../lib/send-key";
import { settledWithLimit } from "../../lib/settled";
import { defineWriteKind, useWrites } from "../writes/write-store";
import { readTableAction, type TableAction, writeTableAction } from "./issues-table-action-storage";
import { WRITES_IN_FLIGHT } from "./issues-table-limits";

export const tableEpicWrite = defineWriteKind<string>({
  name: "issues-table-epic",
  kept: (value): value is string => typeof value === "string",
  landed: (client, write, answer, awaited) => {
    const action = readTableAction(write.detail, write.login);
    if (
      action?.writes.create === write.key &&
      answer &&
      typeof answer === "object" &&
      "key" in answer &&
      typeof answer.key === "string"
    ) {
      writeTableAction(write.detail, write.login, { ...action, target: answer.key });
    }
    if (!awaited || answer === null) {
      void client.invalidateQueries({ queryKey: ["issues", "project", write.detail] });
      void client.invalidateQueries({ queryKey: ["issue-ancestors", write.detail] });
    }
  },
});

export function stepsByWriteKey(writes: TableAction["writes"]): ReadonlyMap<string, string> {
  return new Map(Object.entries(writes).map(([step, key]) => [key, step]));
}

export function useTableRecovery(project: string, report: (text: string) => void) {
  const writes = useWrites();
  const login = useQuery(whoAmIQuery()).data?.login;
  const [action, setAction] = useState(() => readTableAction(project, login));
  const current = useRef(action);
  const alive = useRef(true);
  const reportRef = useRef(report);
  reportRef.current = report;
  const owned = useRef(new Map<number, { issue: string; step?: string; action?: string }>());
  const failed = useRef(new Map<number, string>());
  const remember = useCallback(
    (next: TableAction | undefined) => {
      writeTableAction(project, login, next);
      current.current = next;
      if (alive.current) setAction(next);
    },
    [login, project]
  );
  useEffect(() => {
    alive.current = true;
    current.current = readTableAction(project, login);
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
      const record = readTableAction(project, login);
      if (record?.id === current.current?.id) {
        current.current = record;
        setAction(record);
      }
      if (event.kind === "refused") {
        if (!(event.refusal instanceof ApiError && event.refusal.code === "POSSIBLE_DUPLICATE"))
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
  }, [login, project, writes, remember]);

  const active = (id: string) => alive.current && current.current?.id === id;
  return {
    action,
    current,
    active,
    begin: (record: Omit<TableAction, "id" | "project" | "writes" | "startedAt">) => {
      const next = { ...record, id: newSendKey(), project, startedAt: Date.now(), writes: {} };
      remember(next);
      return next;
    },
    record: (
      steps: Readonly<Record<string, string>>,
      id?: string,
      fields?: Partial<TableAction>
    ) => {
      const held = current.current;
      if (id && held?.id === id && (Object.keys(steps).length || fields))
        remember({ ...held, ...fields, writes: { ...held.writes, ...steps } });
    },
    watch: (key: string, issue: string) => {
      const row = writes.rows().find((value) => value.key === key);
      if (row) owned.current.set(row.id, { ...owned.current.get(row.id), issue });
    },
    settle: async (record: TableAction, resend: (step: string) => boolean, press: WritePress) => {
      const stepOf = stepsByWriteKey(record.writes);
      const rows = writes.rows().filter((row) => stepOf.has(row.key));
      const outcome = (row: (typeof rows)[number]) => {
        const { promise, resolve, reject } = Promise.withResolvers<void>();
        const unsubscribe = writes.onOutcome((event) => {
          if (event.write.id !== row.id) return;
          unsubscribe();
          if (event.kind === "landed") resolve();
          else
            reject(
              event.kind === "refused" ? event.refusal : new Error(`${row.label} was discarded.`)
            );
        });
        return promise;
      };
      const waiting = rows.filter((row) => row.status !== "refused").map(outcome);
      const retried = settledWithLimit(
        rows.filter((row) => {
          const step = stepOf.get(row.key);
          return row.status === "refused" && step !== undefined && resend(step);
        }),
        WRITES_IN_FLIGHT,
        async (row) => {
          const now = writes.rows().find((current) => current.id === row.id);
          if (now === undefined) return;
          if (now.status !== "refused") {
            await outcome(row);
            return;
          }
          const landed = outcome(row);
          actionWriteBegins(press);
          writes.retry(row.id);
          await landed;
        }
      );
      const [, results] = await Promise.all([Promise.all(waiting), retried]);
      const refused = results.find((result) => result.status === "rejected");
      if (refused?.status === "rejected") throw refused.reason;
    },
    refused: (id: string) => {
      const held = current.current;
      if (held?.id !== id) return [];
      const keys = new Set(
        writes.rows().flatMap((row) => (row.status === "refused" ? [row.key] : []))
      );
      return Object.entries(held.writes).flatMap(([step, key]) => (keys.has(key) ? [step] : []));
    },
    discard: (id: string, steps: readonly string[]) => {
      const held = current.current;
      if (held?.id !== id) return;
      const keys = new Set(steps.flatMap((step) => held.writes[step] ?? []));
      for (const row of writes.rows())
        if (row.status === "refused" && keys.has(row.key)) writes.discard(row.id);
    },
    dismiss: () => remember(undefined),
  };
}
