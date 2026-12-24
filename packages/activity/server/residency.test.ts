import { expect, test } from "bun:test";
import { closeSync, fsyncSync, openSync, readFileSync, statfsSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { evictFile, fileResidency } from "./residency";

// A disk directory: pages of a memory file system (tmpfs) cannot leave memory, so there the
// eviction test cannot see anything and is skipped.
const temp = temporaryDirectories("activity-residency");
const tmpfsMagic = 0x01021994;
const onDisk = process.platform === "linux" && statfsSync(tmpdir()).type !== tmpfsMagic;

test.skipIf(!onDisk)(
  "reads how much of a file is in the page cache, before and after an eviction",
  async () => {
    const path = join(await temp(), "model.sqlite");
    await Bun.write(path, new Uint8Array(4 * 1024 * 1024).fill(3));
    const fd = openSync(path, "r");
    fsyncSync(fd);
    closeSync(fd);
    readFileSync(path);
    expect(fileResidency(path)).toBe(1);
    evictFile(path);
    expect(fileResidency(path)).toBeLessThan(0.5);
    readFileSync(path);
    expect(fileResidency(path)).toBe(1);
  }
);

test.skipIf(process.platform !== "linux")("an empty file counts as resident", async () => {
  const path = join(await temp(), "empty.sqlite");
  await Bun.write(path, "");
  expect(fileResidency(path)).toBe(1);
});
