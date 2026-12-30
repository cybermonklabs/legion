import { readFileSync } from "node:fs";

const rows = {
  added: ["A1"],
  waits: ["A2"],
  drift: ["R1", "R2"],
  floor: ["R8"],
  named: ["R9"],
  again: ["R10"],
} as const;

const mustFail: Record<string, readonly string[]> = {
  "base-drift": ["R1/no-round", "R1/no-role-is-asked"],
  "base-floor": ["R8/no-round", "R8/no-role-is-asked"],
  "base-named": ["R9/no-round", "R9/no-role-is-asked"],
  "base-again": ["R10/no-round", "R10/no-role-is-asked"],
  "any-round-drift": ["R1/no-round", "R1/no-role-is-asked"],
  "any-round-floor": ["R8/no-round", "R8/no-role-is-asked"],
  "no-round-added": ["A1/one-round-after-the-plan-version", "A1/added-agent-runs-in-the-new-pod"],
};

export function judge(job: string, log: string, status: number): string[] {
  const problems: string[] = [];
  const at = job.lastIndexOf("-");
  const wanted = rows[job.slice(at + 1) as keyof typeof rows];
  if (!wanted) return [`no job ${job}`];
  const lines = log.split(/\r?\n/).map((line) => line.trim());
  const named = (word: string) =>
    lines.flatMap((line) => {
      const found = new RegExp(`^${word} ([A-Z][0-9]+)/(\\S+?):?(?:\\s|$)`).exec(line);
      return found ? [{ row: found[1] as string, assertion: found[2] as string, line }] : [];
    });
  const ok = named("ok");
  const failed = named("FAIL");
  for (const line of lines) if (line.startsWith("SETUP-FAIL")) problems.push(`the setup failed: ${line}`);
  const complete = lines.filter((line) => line === "OBSERVATIONS-COMPLETE").length;
  if (complete !== 1) problems.push(`OBSERVATIONS-COMPLETE printed ${complete} times, want once`);
  if (!lines.some((line) => line.startsWith("IMAGE-PROBE-STAND-IN runtime=*sandbox.Runtime")))
    problems.push("the log does not show that boot built the real sandbox runtime");
  for (const row of wanted)
    if (![...ok, ...failed].some((found) => found.row === row)) problems.push(`${row} was never judged`);
  const expected = mustFail[job];
  if (!expected) {
    for (const found of failed) problems.push(found.line);
    if (status !== 0) problems.push(`the test program ended with status ${status}`);
    return problems;
  }
  for (const name of expected)
    if (!failed.some((found) => `${found.row}/${found.assertion}` === name)) problems.push(`the control did not fail ${name}, which it must`);
  if (status === 0) problems.push("the control's test program ended with status 0");
  return problems;
}

if (import.meta.main) {
  const [job, file, status] = process.argv.slice(2);
  if (!job || !file || !status) throw new Error("usage: verdict.ts <job> <driver log> <status>");
  const problems = judge(job, readFileSync(file, "utf8"), Number(status));
  for (const problem of problems) console.log(`NOT AS EXPECTED ${problem}`);
  if (problems.length === 0) console.log(`${job}: as expected`);
  process.exit(problems.length === 0 ? 0 : 1);
}
