import { readFileSync, writeFileSync } from "node:fs";
import { basename, join } from "node:path";

const CODELOAD = "https://codeload.github.com/";
const LIMIT_MS = 300_000;
const ATTEMPT_LIMIT_MS = 150_000;
const ATTEMPTS = 5;

type RegistryRow = [string, string, { cpu?: string; libc?: string; os?: string }, string];
type Lock = { packages: Record<string, RegistryRow | [string, object, string] | [string]> };

type Archive = { url: string; integrity: string };

async function download({ url, integrity }: Archive) {
  for (let attempt = 1; ; attempt++) {
    try {
      const response = await fetch(url, { signal: AbortSignal.timeout(ATTEMPT_LIMIT_MS) });
      if (!response.ok) throw new Error(`it answered ${response.status}`);
      const bytes = await response.bytes();
      const got = `sha512-${new Bun.CryptoHasher("sha512").update(bytes).digest("base64")}`;
      if (got !== integrity)
        throw new Error(`its bytes are ${got}, and bun.lock names ${integrity}`);
      return bytes;
    } catch (error) {
      console.error(`${url}, attempt ${attempt} of ${ATTEMPTS}: ${error}`);
      if (attempt === ATTEMPTS) throw error;
      await Bun.sleep(attempt * 1000);
    }
  }
}

async function fetchArchives(lockfile: string, out: string) {
  const { packages } = Bun.JSONC.parse(readFileSync(lockfile, "utf8")) as Lock;
  const archives = new Map<string, Archive>();
  for (const row of Object.values(packages)) {
    const at = row[0].indexOf("@", 1);
    const name = row[0].slice(0, at);
    const source = row[0].slice(at + 1);
    if (row.length === 4) {
      const { cpu = process.arch, libc = "glibc", os = process.platform } = row[2];
      if (cpu !== process.arch || libc !== "glibc" || os !== process.platform) continue;
      const path = `${name}/-/${basename(name)}-${source}.tgz`;
      archives.set(path, { url: `https://registry.npmjs.org/${path}`, integrity: row[3] });
    } else if (row.length === 3 && source.startsWith(CODELOAD)) {
      archives.set(source.slice(CODELOAD.length), { url: source, integrity: row[2] });
    }
  }

  const queue = archives.entries();
  let written = 0;
  setTimeout(() => {
    console.error(
      `${written} of ${archives.size} archives are here after ${LIMIT_MS / 1000} s, the limit`
    );
    process.exit(1);
  }, LIMIT_MS).unref();
  async function worker() {
    for (const [path, archive] of queue) {
      await Bun.write(join(out, path), await download(archive));
      written++;
    }
  }
  await Promise.all(Array.from({ length: 48 }, worker));
}

function serveArchives(archives: string, urlFile: string) {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const path = new URL(request.url).pathname;
      const archive = Bun.file(join(archives, path));
      if (await archive.exists()) return new Response(archive);
      console.error(`no archive ${path}`);
      return new Response("", { status: 404 });
    },
  });
  writeFileSync(urlFile, String(server.url));
}

const [command, source, target, ...rest] = process.argv.slice(2);
if (!source || !target || rest.length > 0 || (command !== "fetch" && command !== "serve"))
  throw new Error("usage: npm-archives.ts fetch <bun.lock> <out> | serve <archives> <url file>");
if (command === "fetch") await fetchArchives(source, target);
else serveArchives(source, target);
