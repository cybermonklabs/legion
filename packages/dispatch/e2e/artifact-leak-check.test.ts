import { afterAll, describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { deflateRawSync, gzipSync } from "node:zlib";

const check = join(import.meta.dir, "acceptance/artifact-leak-check.ts");
const scratch = mkdtempSync(join(tmpdir(), "artifact-leak-check-"));
afterAll(() => rmSync(scratch, { force: true, recursive: true }));

const forbidden = join(scratch, "forbidden.txt");
writeFileSync(forbidden, "prod-host.example\n");
const LEAK = "a request went to prod-host.example at noon";
const CLEAN = "a request went to 127.0.0.1 at noon";

function crc32(bytes: Buffer): number {
  let crc = 0xffffffff;
  for (const byte of bytes) {
    crc ^= byte;
    for (let bit = 0; bit < 8; bit += 1) crc = crc & 1 ? (crc >>> 1) ^ 0xedb88320 : crc >>> 1;
  }
  return (crc ^ 0xffffffff) >>> 0;
}

function zip(entries: readonly { name: string; content: Buffer; deflate: boolean }[]): Buffer {
  const locals: Buffer[] = [];
  const directory: Buffer[] = [];
  let offset = 0;
  for (const { name, content, deflate } of entries) {
    const data = deflate ? deflateRawSync(content) : content;
    const nameBytes = Buffer.from(name, "utf8");
    const local = Buffer.alloc(30);
    local.writeUInt32LE(0x04034b50, 0);
    local.writeUInt16LE(20, 4);
    local.writeUInt16LE(deflate ? 8 : 0, 8);
    local.writeUInt32LE(crc32(content), 14);
    local.writeUInt32LE(data.length, 18);
    local.writeUInt32LE(content.length, 22);
    local.writeUInt16LE(nameBytes.length, 26);
    const central = Buffer.alloc(46);
    central.writeUInt32LE(0x02014b50, 0);
    central.writeUInt16LE(20, 4);
    central.writeUInt16LE(20, 6);
    central.writeUInt16LE(deflate ? 8 : 0, 10);
    central.writeUInt32LE(crc32(content), 16);
    central.writeUInt32LE(data.length, 20);
    central.writeUInt32LE(content.length, 24);
    central.writeUInt16LE(nameBytes.length, 28);
    central.writeUInt32LE(offset, 42);
    locals.push(local, nameBytes, data);
    directory.push(central, nameBytes);
    offset += local.length + nameBytes.length + data.length;
  }
  const directoryBytes = Buffer.concat(directory);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(entries.length, 8);
  end.writeUInt16LE(entries.length, 10);
  end.writeUInt32LE(directoryBytes.length, 12);
  end.writeUInt32LE(offset, 16);
  return Buffer.concat([...locals, directoryBytes, end]);
}

function tarGz(name: string, content: Buffer): Buffer {
  const header = Buffer.alloc(512);
  header.write(name, 0, "utf8");
  header.write("0000644\0", 100, "latin1");
  header.write("0000000\0", 108, "latin1");
  header.write("0000000\0", 116, "latin1");
  header.write(`${content.length.toString(8).padStart(11, "0")}\0`, 124, "latin1");
  header.write("00000000000\0", 136, "latin1");
  header.write("0", 156, "latin1");
  header.write("ustar\0", 257, "latin1");
  header.write("00", 263, "latin1");
  header.fill(0x20, 148, 156);
  let sum = 0;
  for (const byte of header) sum += byte;
  header.write(`${sum.toString(8).padStart(6, "0")}\0 `, 148, "latin1");
  const padding = Buffer.alloc((512 - (content.length % 512)) % 512);
  return gzipSync(Buffer.concat([header, content, padding, Buffer.alloc(1024)]));
}

async function scan(name: string, bytes: Buffer) {
  const path = join(scratch, name);
  writeFileSync(path, bytes);
  const child = Bun.spawn([process.execPath, check, "--forbidden", forbidden, path], {
    stderr: "pipe",
    stdout: "pipe",
  });
  const [code, stdout] = await Promise.all([child.exited, new Response(child.stdout).text()]);
  return { code, stdout };
}

describe("the artifact leak check reads inside compressed members", () => {
  test.each([
    [
      "a deflated zip entry",
      (text: string) => zip([{ content: Buffer.from(text), deflate: true, name: "page.html" }]),
    ],
    [
      "a stored zip entry",
      (text: string) => zip([{ content: Buffer.from(text), deflate: false, name: "page.html" }]),
    ],
    [
      "a gzipped file inside a zip entry",
      (text: string) =>
        zip([{ content: gzipSync(Buffer.from(text)), deflate: false, name: "log.gz" }]),
    ],
  ] as const)(
    "finds a forbidden string in %s, and nothing in the same file without it",
    async (what, build) => {
      const name = `${what.replaceAll(" ", "-")}.zip`;
      const leaked = await scan(name, build(LEAK));
      expect(leaked.stdout).toContain("forbidden 1");
      expect(leaked.code).toBe(1);
      const clean = await scan(`clean-${name}`, build(CLEAN));
      expect(clean.stdout).toContain("no finding");
      expect(clean.code).toBe(0);
    }
  );

  test("finds a forbidden string in a gzipped member of a tar.gz, and nothing without it", async () => {
    const leaked = await scan(
      "leaked.tar.gz",
      tarGz("console.log.gz", gzipSync(Buffer.from(LEAK)))
    );
    expect(leaked.stdout).toContain("1 file");
    expect(leaked.stdout).toContain("forbidden 1");
    expect(leaked.code).toBe(1);
    const clean = await scan("clean.tar.gz", tarGz("console.log.gz", gzipSync(Buffer.from(CLEAN))));
    expect(clean.stdout).toContain("no finding");
    expect(clean.code).toBe(0);
  });
});
