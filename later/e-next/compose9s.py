
f = "host-records-agent.ts"
t = g(f)
t = one(t, """import { existsSync, mkdirSync, openSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { createConnection, type Socket } from "node:net";
""", """import {
  existsSync,
  lstatSync,
  mkdirSync,
  openSync,
  readdirSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { createConnection, createServer, type Socket } from "node:net";
""")
t = one(t, """const runtimeDirectory = existsSync(memory) ? `${memory}/session` : `${root}/runtime`;
""", """/** How many links the file system reports for a socket in the directory. Claude Code takes only one. */
const socketLinks = async (directory: string): Promise<number> => {
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  const path = `${directory}/links.sock`;
  const server = createServer();
  await new Promise<void>((resolve, reject) => {
    server.once("error", reject);
    server.listen(path, resolve);
  });
  const { nlink } = lstatSync(path);
  await new Promise<void>((resolve) => server.close(() => resolve()));
  rmSync(path, { force: true });
  return nlink;
};
const sockets: Record<string, number> = {};
let runtimeDirectory = `${root}/runtime`;
if (existsSync(memory)) {
  for (const directory of [
    runtimeDirectory,
    `${memory}/session`,
    "/tmp/host-records",
    "/dev/shm/host-records",
  ])
    sockets[directory] = await socketLinks(directory);
  const single = Object.keys(sockets).find((directory) => sockets[directory] === 1);
  if (single === undefined)
    throw new Error(`No directory of this pod gives a socket one link: ${JSON.stringify(sockets)}`);
  runtimeDirectory = single;
}
""")
t = one(t, "console.log(JSON.stringify({ ready: true, pid: child.pid, port: server.port, session }));",
           "console.log(\n  JSON.stringify({ ready: true, pid: child.pid, port: server.port, session, runtimeDirectory, sockets })\n);")
n9[LB + f] = t
