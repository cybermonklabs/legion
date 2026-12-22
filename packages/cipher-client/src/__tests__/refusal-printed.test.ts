import { expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const moduleDirectory = temporaryDirectories("refusal-printed", { root: bunModuleRoot() });

// The policy's own refusal prints as the broker wrote it, and a broker can echo the subject token
// in it. A host prints the error itself, not only its reason line: pi-envoy's console.warn of the
// error, and Bun's print of an uncaught one. The error's own text is scrubbed where it is made, so
// neither print carries the token (#4140, S1 at cb4949936a).
const LIBRARY =
  "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed.";
// The broker's own audience refusal, its slot filled with the subject token it was sent.
const refusalEchoing = (subject: string) =>
  `${LIBRARY} The subject token was refused: the subject token was not minted for ${subject}, which is the audience this broker accepts from https://kubernetes.default.svc.`;

async function printRefusal(mode: "warning" | "uncaught") {
  const subject = `eyJ${randomBytes(48).toString("base64url")}`;
  const script = join(moduleDirectory(), "print.ts");
  // Bun prints source lines around an uncaught throw. Pass the canary in the environment.
  await writeFile(
    script,
    [
      `import { holdSecret } from ${JSON.stringify(join(import.meta.dir, "../../../contracts/src/held-secrets.ts"))};`,
      `import { BrokerRefusedError } from ${JSON.stringify(join(import.meta.dir, "../token-errors.ts"))};`,
      'const subject = holdSecret(process.env.REFUSAL_SUBJECT ?? "");',
      `const refusal = new BrokerRefusedError(400, "invalid_request", ${JSON.stringify(refusalEchoing("SUBJECT"))}.replace("SUBJECT", subject), "probe");`,
      mode === "warning"
        ? `console.warn("envoy: the session's token was not traded", refusal);`
        : "throw refusal;",
    ].join("\n")
  );
  const run = Bun.spawnSync(["bun", script], {
    stdout: "pipe",
    stderr: "pipe",
    env: { ...process.env, REFUSAL_SUBJECT: subject },
  });
  return {
    exitCode: run.exitCode,
    stdout: run.stdout.toString(),
    stderr: run.stderr.toString(),
    canary: subject.slice(0, 20),
  };
}

test("a refusal echoing the subject token prints none of it through console.warn", async () => {
  const { exitCode, stdout, stderr, canary } = await printRefusal("warning");
  expect(exitCode).toBe(0);
  expect(stdout).toBe("");
  expect(stderr).toContain("the subject token was not minted for <withheld>");
  expect(stderr).not.toContain(canary);
});

test("a refusal echoing the subject token, thrown and uncaught, prints none of it", async () => {
  const { exitCode, stdout, stderr, canary } = await printRefusal("uncaught");
  expect(exitCode).not.toBe(0);
  expect(stderr).toContain("BrokerRefusedError");
  expect(stdout + stderr).not.toContain(canary);
});
