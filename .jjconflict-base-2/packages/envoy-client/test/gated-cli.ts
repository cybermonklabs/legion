import { closeSync, existsSync, openSync, renameSync, watch, writeFileSync } from "node:fs";
import { constants } from "node:os";
import { join } from "node:path";

const { GATED_CLI_DIR: gates = "" } = process.env;

function claimNumber(dir: string): number {
  for (let n = 1; ; n++) {
    try {
      closeSync(openSync(join(dir, `${n}.started`), "wx"));
      return n;
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "EEXIST") throw error;
    }
  }
}

function released(dir: string): Promise<void> {
  const release = join(dir, "release");
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  const watcher = watch(dir, () => {
    if (existsSync(release)) resolve();
  });
  watcher.on("error", reject);
  if (existsSync(release)) resolve();
  return promise.finally(() => watcher.close());
}

function writeWhole(file: string, text: string): void {
  writeFileSync(`${file}.part`, text);
  renameSync(`${file}.part`, file);
}

async function main(argv: readonly string[]): Promise<number> {
  if (gates === "" || argv.length === 0) {
    console.error("gated-cli: use GATED_CLI_DIR=<dir> bun gated-cli.ts COMMAND [ARGS...]");
    return 2;
  }
  const n = claimNumber(gates);
  if (n > 1) {
    writeWhole(join(gates, `${n}.waiting`), "");
    await released(gates);
  }
  const child = Bun.spawn([...argv], { stdin: "inherit", stdout: "inherit", stderr: "inherit" });
  await child.exited;
  const signal = child.signalCode;
  const killedBy =
    typeof signal === "number" ? signal : signal === null ? 0 : (constants.signals[signal] ?? 0);
  const status = child.exitCode ?? 128 + killedBy;
  writeWhole(join(gates, `${n}.exit`), `${status}\n`);
  return status;
}

process.exit(await main(process.argv.slice(2)));
