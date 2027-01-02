import { dispatchCommandUserAgent, runDispatchCli } from "../src/dispatch-cli";
import { readFileText } from "../src/dispatch-file-text";
import { exitProcess } from "../src/process-exit";

const code = await runDispatchCli(Bun.argv.slice(2), process.env, {
  stdout: (text) => {
    process.stdout.write(text);
  },
  stdoutWritten: (text) => {
    const { promise, reject, resolve } = Promise.withResolvers<void>();
    process.stdout.once("error", reject);
    process.stdout.write(text, (error) => {
      process.stdout.off("error", reject);
      if (error) reject(error);
      else resolve();
    });
    return promise;
  },
  stdoutBytes: (bytes) => {
    process.stdout.write(bytes);
  },
  stderr: (text) => {
    process.stderr.write(text);
  },
  terminal: process.stdout.isTTY,
  readText: readFileText,
  cwd: process.cwd(),
  userAgent: dispatchCommandUserAgent(import.meta.url),
});
await exitProcess(code);
