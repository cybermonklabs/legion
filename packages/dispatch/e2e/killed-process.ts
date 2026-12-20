/** What a row that SIGKILLs a Dispatch process owes the rows after it: the registry as a stopped
 *  process would have left it, and the process started again. */
import { restoreProcesses } from "./process-control";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect } from "./test";

/** The registered processes live by the registry's own rule, a heartbeat within
 *  `processes.LiveWindow` (15 s): what a row reads just before it kills one. */
export async function liveProcesses(): Promise<string[]> {
  return (
    await sql(
      `select instance from server_processes where heartbeat_at > now() - interval '15 seconds' order by instance`
    )
  )
    .split("\n")
    .filter((row) => row !== "");
}

/** Deletes the registry rows of the process a row SIGKILLed, then starts it again, so the stack
 *  goes to the next row with the two registered live processes it had. A killed process runs no
 *  deregister (`processes.Registration.Deregister`), so its row would stay until the prune loop's
 *  ten-minute age (`processes.PruneAge`) beside the A the next reset starts, and a later row that
 *  counts the registry (schema-switch.multiprocess.e2e.ts) would read three rows. Of the processes
 *  live at the kill (`liveProcesses`), the killed one is the one whose heartbeat stops: the other
 *  stamps its row again within one `processes.HeartbeatInterval` (5 s), the killed one never does.
 *  `killedAt` is the database's clock just after the kill. The delete is
 *  `processes.deregisterStatement`'s, the rows a process deletes when it stops itself. */
export async function forgetKilledProcess(
  liveAtKill: readonly string[],
  killedAt: string
): Promise<void> {
  const candidates = liveAtKill.map(sqlLiteral).join(", ");
  let beating: string[] = [];
  await expect
    .poll(
      async () => {
        beating = (
          await sql(
            `select instance from server_processes where instance in (${candidates}) and heartbeat_at > ${sqlLiteral(killedAt)}::timestamptz`
          )
        )
          .split("\n")
          .filter((row) => row !== "");
        return beating.length;
      },
      {
        message: "every process live at the kill but the killed one stamped its heartbeat after it",
        timeout: 30_000,
      }
    )
    .toBe(liveAtKill.length - 1);
  const killed = liveAtKill.filter((instance) => !beating.includes(instance));
  expect(killed, "one registered process stopped its heartbeat at the kill").toHaveLength(1);
  await sql(`with removed as (
      delete from server_processes where instance = ${sqlLiteral(killed[0] ?? "")}::uuid
      returning instance
    ), ranks as (
      delete from server_process_rank_lock_order r using removed where r.instance = removed.instance
    ), keywords as (
      delete from server_process_keyword_spec_vectors k using removed where k.instance = removed.instance
    ), specs as (
      delete from server_process_issue_spec_search s using removed where s.instance = removed.instance
    ), flushes as (
      delete from server_process_batched_flush f using removed where f.instance = removed.instance
    ), documents as (
      delete from server_process_document_search_chunks c using removed where c.instance = removed.instance
    )
    delete from server_process_excerpts_owed_by_document e using removed where e.instance = removed.instance`);
  await restoreProcesses();
}
