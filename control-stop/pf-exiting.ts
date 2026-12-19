/** pf-exiting.ts: what this machine's /proc shows of a process on its way out. Each round starts
 *  a child that fills PF_EXITING_MB MiB and exits, and reads its /proc/<pid>/stat and environ in a
 *  synchronous loop, so the runtime cannot reap it, until its state reads Z or it is gone. Prints
 *  one PFEXIT line per round: each distinct (state, field 9 flags, environ bytes) in order, with the
 *  milliseconds since the loop began, and the first whole stat line read with flag 0x4 set and a
 *  state other than Z. */
import { readFileSync } from "node:fs";

const rounds = Number(process.env.PF_EXITING_ROUNDS ?? "5");
const mb = Number(process.env.PF_EXITING_MB ?? "600");

for (let round = 1; round <= rounds; round++) {
  const child = Bun.spawn(
    [process.execPath, "-e", `const b = Buffer.alloc(${mb} * 1024 * 1024, 1); process.exit(b[0] - 1)`],
    { stdout: "ignore", stderr: "inherit" }
  );
  const seen: string[] = [];
  let last = "";
  let exitingLine = "";
  const since = performance.now();
  for (;;) {
    let stat: string;
    try {
      stat = readFileSync(`/proc/${child.pid}/stat`, "utf8");
    } catch {
      seen.push("gone");
      break;
    }
    const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
    let environ: string;
    try {
      environ = String(readFileSync(`/proc/${child.pid}/environ`).length);
    } catch (error) {
      environ = error instanceof Error && "code" in error ? String(error.code) : "error";
    }
    const state = fields[0] ?? "?";
    const flags = Number(fields[6]);
    if (exitingLine === "" && (flags & 0x4) !== 0 && state !== "Z") exitingLine = stat.trim();
    const key = `${state} flags=${flags} environ=${environ}`;
    if (key !== last) {
      seen.push(`${(performance.now() - since).toFixed(1)}ms ${key}`);
      last = key;
    }
    if (state === "Z") break;
    if (performance.now() - since > 120_000) {
      seen.push("120 s passed");
      break;
    }
  }
  await child.exited;
  console.log(`PFEXIT round ${round}: ${seen.join(" | ")}`);
  console.log(`PFEXIT round ${round} exiting stat: ${exitingLine || "none read"}`);
}
