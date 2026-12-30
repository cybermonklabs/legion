import { expectTimeout } from "./expect-timeout";
import { deleteProcessRegistration, restoreProcesses } from "./process-control";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect } from "./test";

export async function liveProcesses(): Promise<string[]> {
  return (
    await sql(
      `select instance from server_processes where heartbeat_at > now() - interval '15 seconds' order by instance`
    )
  )
    .split("\n")
    .filter((row) => row !== "");
}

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
        timeout: expectTimeout,
      }
    )
    .toBe(liveAtKill.length - 1);
  const killed = liveAtKill.filter((instance) => !beating.includes(instance));
  expect(killed, "one registered process stopped its heartbeat at the kill").toHaveLength(1);
  await deleteProcessRegistration(killed[0] ?? "");
  await restoreProcesses();
}
