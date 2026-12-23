/**
 * The child goSpawnSync runs (`bun go-tee.ts <kept> <cwd> <arg>...`; go-command.ts says why):
 * runs `go <arg>...` in <cwd>. Its standard input is a frame: a line with the byte length of a
 * JSON object, that object, which is go's whole environment, and then go's own standard input,
 * which is none where nothing follows. go's standard output is this process's, and its standard
 * error goes to this process's and to the file <kept>. It exits with go's status, or 128 + n where
 * signal n ended go; where go does not start, it writes why to both and exits 127, as a shell
 * does.
 *
 * It runs only when bun runs it (`import.meta.main`): a module that imported it would otherwise
 * read its own standard input as a frame and start go.
 */
import { constants } from "node:os";

if (import.meta.main) {
  const [kept = "", cwd = "", ...args] = process.argv.slice(2);
  const input = await Bun.stdin.bytes();
  const newline = input.indexOf(0x0a);
  const end = newline + 1 + Number(new TextDecoder().decode(input.subarray(0, newline)));
  const env = JSON.parse(new TextDecoder().decode(input.subarray(newline + 1, end)));
  const stdin = input.subarray(end);
  const go = await (async () => {
    try {
      return Bun.spawn(["go", ...args], {
        cwd,
        env,
        stdin: stdin.length === 0 ? "ignore" : stdin,
        stdout: "inherit",
        stderr: "pipe",
      });
    } catch (error) {
      const why = `go did not start: ${error instanceof Error ? error.message : String(error)}\n`;
      await Bun.write(kept, why);
      process.stderr.write(why);
      return process.exit(127);
    }
  })();
  const file = Bun.file(kept).writer();
  for await (const chunk of go.stderr) {
    process.stderr.write(chunk);
    file.write(chunk);
  }
  await file.end();
  const status = await go.exited;
  process.exit(go.signalCode === null ? status : 128 + constants.signals[go.signalCode]);
}
