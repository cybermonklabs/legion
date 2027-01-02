// The removal of what the store renames into trash/: each entry goes by one `rm -rf` child process, one at a time. A
// recursive removal in this process (fs.rm) queues an operation per file on libuv's thread pool, whose 4 threads also
// run every DNS lookup and asynchronous file read of the service: at a start with 108 leftovers, about 800k files, the
// lookups took 4.6-7.4 s for 195 s, two build Jobs failed to be created and /v1/status listed no repository (F12). A
// child process uses none of that pool. What a crash cuts off stays in trash/, and the next start removes it.
import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";

function removeWhole(target) {
  return new Promise((resolve) => {
    const child = spawn("rm", ["-rf", "--", target], { stdio: "ignore" });
    child.once("error", resolve); // no rm: the entry stays for the next emptying
    child.once("close", resolve);
  });
}

// empty() removes every entry of dir, after the removals asked for before it; it resolves when its own pass ends, so
// every entry dir held when it was called is gone then, unless rm failed on it. It never rejects.
export function createEmptier(dir) {
  let tail = Promise.resolve();
  return function empty() {
    tail = tail.then(async () => {
      let names = [];
      try {
        names = fs.readdirSync(dir);
      } catch {}
      for (const name of names) await removeWhole(path.join(dir, name));
    });
    return tail;
  };
}
